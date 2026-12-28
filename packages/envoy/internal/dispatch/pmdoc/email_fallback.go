package pmdoc

import (
	"cmp"
	"errors"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"
)

const maxEmailFallbackRounds = 4

type fallbackTier int

const (
	noFallback fallbackTier = iota
	baseLinksTier
	baseReadingTier
	baseStoredTier
)

// FallBackEmailLinks is doc as a write stores it where the renderer cannot write doc so that it
// reads back (R4 of INFRA-4224): where doc's rendering reads back as doc as written (asWritten,
// as documentMisread compares them), doc is answered itself, uncopied, with changed false.
// Otherwise the first of the fallback's tiers (fallbackTier) that gives a tree the write stores
// answers it. The rule's reading of `b-_www.@example.com./bob-smith@example.com` leaves
// `smith@example.com` unlinked, but the renderer writes the earlier email link explicit, and after
// an explicit link the rule links `smith@example.com`, so no spelling of that tree reads back; the
// first tier gives it the base's link there.
//
// No writer's markdown stands behind a live document's tree, so the second tier reads the tree's
// rendering with the base's links, keeping each block of doc with its id and attributes and taking
// that reading's inline nodes only for a textblock that reads back otherwise and whose text holds
// an `@` (withBaseReading), each mark the rendering does not write, a comment's anchor, laid over
// the same text there (carryUnwrittenMarks), so no tier drops one. The third tier stores that
// tree, or doc itself where every textblock that reads back otherwise already holds the base's
// reading: then doc is answered with changed false, and the write stores doc's rendering. A doc
// whose text holds no `@` takes no tier (fallBack).
//
// Where no tier gives a tree the write stores, doc is answered unchanged with changed false, and a
// write refuses it (documentMisread). doc is never written; the tree answered shares its nodes
// wherever they are unchanged. err is the refusal of doc's own rendering or read-back, or any
// error but a refusal (ErrSchema) in a later step, which is this package's bug.
func FallBackEmailLinks(doc *Node) (tree *Node, changed bool, err error) {
	read, err := readBackWritten(doc, maxSpanCells)
	if err != nil {
		return doc, false, err
	}
	return fallBackEmailLinksRead(doc, read)
}

// FallBackEmailLinksRendered is FallBackEmailLinks of doc whose rendering, as Render writes it, is
// rendering, for a caller that rendered doc already: it reads that rendering back rather than
// rendering doc again.
func FallBackEmailLinksRendered(doc *Node, rendering string) (tree *Node, changed bool, err error) {
	read, err := readStored(doc, rendering)
	if err != nil {
		return doc, false, err
	}
	return fallBackEmailLinksRead(doc, read)
}

func fallBackEmailLinksRead(doc *Node, read WrittenReadBack) (*Node, bool, error) {
	tree, _, err := fallBackLive(doc, read)
	return tree, tree != doc, err
}

func fallBackLive(doc *Node, read WrittenReadBack) (*Node, fallbackTier, error) {
	if readsBackAsWritten(doc, read.Tree) {
		return doc, noFallback, nil
	}
	stale := sync.OnceValues(func() (staleMisreads, error) { return staleMisreadsFrom(doc, read.Tree), nil })
	judge := misreadJudge(stale)
	reading := func(base *Node) (*Node, error) { return withBaseReading(doc, read.Tree, base), nil }
	keep := liveKeep{doc: doc, read: read, backs: readTextblocks(doc, read.Tree)}
	tree, tier, _, err := fallBack(doc, read, reading, keep.keep, judge, judge)
	return tree, tier, err
}

func readTextblocks(tree, back *Node) map[*Node]*Node {
	var triples []textblockReadings
	if !pairTextblocks(tree, back, back, &triples) {
		return nil
	}
	read := make(map[*Node]*Node, len(triples))
	for _, triple := range triples {
		read[triple.tree] = triple.back
	}
	return read
}

type liveKeep struct {
	doc   *Node
	read  WrittenReadBack
	backs map[*Node]*Node
}

func (k liveKeep) keep(tree *Node) (*Node, *WrittenReadBack, error) {
	drops := wholeDrops(k.doc, tree, k.backs)
	for len(drops) > 0 {
		kept := withoutDrops(k.doc, tree, drops)
		read, backs := k.read, k.backs
		if kept != k.doc {
			var err error
			if read, err = readBackWritten(kept, maxSpanCells); err != nil {
				return tree, nil, notRefusal(err)
			}
			backs = readTextblocks(kept, read.Tree)
		}
		keptOf := map[*Node]*Node{}
		changedTextblocks(k.doc, kept, func(room, changed *Node) { keptOf[room] = changed })
		restored := false
		for room, drop := range drops {
			textblock := room
			if changed, ok := keptOf[room]; ok {
				textblock = changed
			}
			var reread []EmailLink
			if back, ok := backs[textblock]; ok {
				if inlineEqual(asWritten(textblock).Children, back.Children) {
					continue
				}
				reread = emailLinksRead(textblock, back)
			}
			held := slices.DeleteFunc(slices.Clone(drop), func(link EmailLink) bool { return !slices.Contains(reread, link) })
			restored = restored || len(held) < len(drop)
			if len(held) == 0 {
				delete(drops, room)
			} else {
				drops[room] = held
			}
		}
		if !restored {
			return kept, &read, nil
		}
	}
	return tree, nil, nil
}

func wholeDrops(doc, tree *Node, backs map[*Node]*Node) map[*Node][]EmailLink {
	var drops map[*Node][]EmailLink
	changedTextblocks(doc, tree, func(room, repaired *Node) {
		var links []EmailLink
		if back, ok := backs[room]; ok {
			links = emailLinksRead(room, back)
		} else {
			links = EmailLinksInText(room)
		}
		if added := wholeLinksAdded(room, repaired, links); len(added) > 0 {
			if drops == nil {
				drops = map[*Node][]EmailLink{}
			}
			drops[room] = added
		}
	})
	return drops
}

func withoutDrops(doc, tree *Node, drops map[*Node][]EmailLink) *Node {
	inline := map[*Node][]*Node{}
	changedTextblocks(doc, tree, func(room, repaired *Node) {
		if kept := withoutLinksOver(repaired.Children, drops[room]); !inlineEqual(kept, room.Children) {
			inline[room] = kept
		}
	})
	if len(inline) == 0 {
		return doc
	}
	return withInline(doc, inline)
}

func changedTextblocks(doc, tree *Node, visit func(room, changed *Node)) {
	if doc == tree || doc.Type != tree.Type {
		return
	}
	if isTextblock(doc.Type) {
		visit(doc, tree)
		return
	}
	if len(doc.Children) != len(tree.Children) {
		return
	}
	for index, child := range doc.Children {
		changedTextblocks(child, tree.Children[index], visit)
	}
}

func wholeLinksAdded(room, repaired *Node, links []EmailLink) []EmailLink {
	if !slices.ContainsFunc(links, func(link EmailLink) bool { return link.Whole }) || inlineText(room.Children) != inlineText(repaired.Children) {
		return nil
	}
	var added []EmailLink
	eachLinkRun(repaired.Children, func(from, to int, href string, _ []*Node) {
		link := EmailLink{From: from, To: to, Href: href, Whole: true}
		if !holdsLinkWithin(room.Children, from, to) && slices.Contains(links, link) {
			added = append(added, link)
		}
	})
	return added
}

func eachLinkRun(nodes []*Node, visit func(from, to int, href string, run []*Node)) {
	offset := 0
	for index := 0; index < len(nodes); {
		link := linkMarkOf(nodes[index])
		end, next := offset+inlineLength(nodes[index]), index+1
		for link != nil && next < len(nodes) && sameLink(link, linkMarkOf(nodes[next])) {
			end += inlineLength(nodes[next])
			next++
		}
		if link != nil {
			visit(offset, end, attrsOf[LinkAttrs](link.Attrs.Core).Href.Value(), nodes[index:next])
		}
		offset, index = end, next
	}
}

func withoutLinksOver(nodes []*Node, drop []EmailLink) []*Node {
	if len(drop) == 0 {
		return nodes
	}
	off := map[*Node]bool{}
	eachLinkRun(nodes, func(from, to int, href string, run []*Node) {
		if slices.ContainsFunc(drop, func(link EmailLink) bool { return link.From == from && link.To == to && link.Href == href }) {
			for _, node := range run {
				off[node] = true
			}
		}
	})
	out := make([]*Node, 0, len(nodes))
	for _, node := range nodes {
		if off[node] {
			node = &Node{Type: node.Type, Attrs: node.Attrs, Text: node.Text, Marks: withoutMark(slices.Clone(node.Marks), "link"), Children: node.Children}
		}
		out = appendJoined(out, node)
	}
	return out
}

func appendJoined(nodes []*Node, node *Node) []*Node {
	if last := len(nodes) - 1; node.Type == "text" && last >= 0 && nodes[last].Type == "text" && marksEqual(sortedMarks(nodes[last].Marks), sortedMarks(node.Marks)) {
		joined := *nodes[last]
		joined.Text += node.Text
		nodes[last] = &joined
		return nodes
	}
	return append(nodes, node)
}

func inlineLength(node *Node) int {
	if node.Type == "text" {
		return len(node.Text)
	}
	return len(objectReplacement)
}

func readsBackJudge(next, back *Node) (bool, error) {
	return readsBackAsWritten(next, back), nil
}

func misreadJudge(stale func() (staleMisreads, error)) func(next, back *Node) (bool, error) {
	return func(next, back *Node) (bool, error) {
		left, err := misreadSince(next, back, nil, stale)
		return left.reason == "", err
	}
}

func fallBack(doc *Node, read WrittenReadBack, reading func(base *Node) (*Node, error), keep func(tree *Node) (*Node, *WrittenReadBack, error), done, stored func(next, back *Node) (bool, error)) (*Node, fallbackTier, WrittenReadBack, error) {
	if !TextHoldsAt(doc) {
		return doc, noFallback, read, nil
	}
	base, err := parseRenderingAsBase(read.Markdown)
	if err != nil {
		return doc, noFallback, read, notRefusal(err)
	}
	tree, back, treeBase := doc, read, base
	var docBacks map[*Node]*Node
	for round := range maxEmailFallbackRounds {
		if round > 0 {
			if treeBase, err = parseRenderingAsBase(back.Markdown); err != nil {
				if errors.Is(err, ErrSchema) {
					break
				}
				return doc, noFallback, read, err
			}
		}
		next, ok := withBaseLinks(tree, back.Tree, treeBase)
		if !ok {
			break
		}
		if round == 0 {
			docBacks = readTextblocks(doc, read.Tree)
		}
		if drops := wholeDrops(doc, next, docBacks); len(drops) > 0 {
			if trimmed := withoutDrops(doc, next, drops); trimmed != doc {
				if trimmedRead, err := readBackWritten(trimmed, maxSpanCells); err != nil {
					if err := notRefusal(err); err != nil {
						return doc, noFallback, read, err
					}
				} else if finished, err := done(trimmed, trimmedRead.Tree); err != nil {
					return doc, noFallback, read, err
				} else if finished && differsInLinksAlone(doc, trimmed) {
					return trimmed, baseLinksTier, trimmedRead, nil
				}
			}
		}
		kept, keptRead := next, (*WrittenReadBack)(nil)
		if keep != nil {
			if kept, keptRead, err = keep(next); err != nil {
				return doc, noFallback, read, err
			}
			if kept == doc {
				break
			}
		}
		if keptRead != nil {
			back = *keptRead
		} else if back, err = readBackWritten(kept, maxSpanCells); err != nil {
			if errors.Is(err, ErrSchema) {
				break
			}
			return doc, noFallback, read, err
		}
		finished, err := done(next, back.Tree)
		if err == nil && !finished && kept != next {
			finished, err = done(kept, back.Tree)
		}
		if err != nil {
			return doc, noFallback, read, err
		}
		if finished && differsInLinksAlone(doc, kept) {
			return kept, baseLinksTier, back, nil
		}
		if finished {
			break
		}
		tree = kept
	}
	whole, err := reading(base)
	if err != nil {
		return doc, noFallback, read, err
	}
	if whole == nil || !differsInLinksAlone(doc, whole) {
		return doc, noFallback, read, nil
	}
	kept, keptRead := whole, (*WrittenReadBack)(nil)
	if keep != nil && whole != doc {
		if kept, keptRead, err = keep(whole); err != nil {
			return doc, noFallback, read, err
		}
	}
	wholeBack, wholeBase := read, base
	if kept != doc {
		if keptRead != nil {
			wholeBack = *keptRead
		} else if wholeBack, err = readBackWritten(kept, maxSpanCells); err != nil {
			return doc, noFallback, read, notRefusal(err)
		}
		finished, err := done(whole, wholeBack.Tree)
		if err == nil && !finished && kept != whole {
			finished, err = done(kept, wholeBack.Tree)
		}
		if err != nil {
			return doc, noFallback, read, err
		}
		if finished {
			return kept, baseReadingTier, wholeBack, nil
		}
		if wholeBase, err = parseRenderingAsBase(wholeBack.Markdown); err != nil {
			return doc, noFallback, read, notRefusal(err)
		}
	}
	finished, err := stored(whole, readBackEither(whole, wholeBack.Tree, wholeBase))
	if err != nil {
		return doc, noFallback, read, err
	}
	if !finished {
		return doc, noFallback, read, nil
	}
	return kept, baseStoredTier, wholeBack, nil
}

func notRefusal(err error) error {
	if errors.Is(err, ErrSchema) {
		return nil
	}
	return err
}

// FallBackMisread is after, the tree an edit over before leaves, as the edit stores it, and the
// misread newMisread names in it, "" where none is left. Where after reads back otherwise in a way
// before did not, it is the tree of the first of the fallback's tiers (fallbackTier) that leaves
// no such misread, so a block that read back otherwise before the edit is still not the edit's;
// the third tier's tree is one whose blocks the rule reads otherwise each read back, under the
// base reader, as before did not read them otherwise (misreadSince over readBackEither). Where no
// tier gives one, after is answered with its misread. err is any error but a refusal, which is
// this package's bug.
//
// An edit carries its writer's markdown (an insert's markdown, a replace's with, an accepted
// suggestion's text), so its second tier is that markdown's reading by the base reader, as an
// upload's is (writtenAsBase), not the base reader's reading of after's rendering, which the live
// path takes: written is the tree the same edit over before leaves with the base reader's reading
// of its markdown (ParseFragmentAsBase, ParseInlineAsBase) in place of the rule's, asked only where
// the second tier is tried. Each textblock of after that reading holds otherwise takes its inline
// nodes, with after's anchors laid over the same text (withReading). So an edit of a text stores
// what an upload of the edited document's text stores (R1 of INFRA-4848).
func FallBackMisread(before, after *Node, written func() (*Node, error)) (tree *Node, misread string, err error) {
	tree, found, err := fallBackMisread(before, after, written, maxSpanCells)
	return tree, found.reason, err
}

// FallBackMisreadWrite is FallBackMisread for a write into a document: the tree the write stores,
// or the write's refusal. Its judge (newMisread) reads both documents back as renderSpanless
// writes them. An insert checks its write with it once for each operation of a batch, and a batch
// holds as many as a request carries, where a budget of span cells for each read-back would let
// one batch spend two for every operation. An insert writes markdown, which carries no span,
// between blocks no table holds - the document's, a typed block's, a list item's, a blockquote's
// or a list's children (ValidDocument.BlockBoundary, ValidDocument.ListBoundary) - so it changes
// no table, and every table reads back the same way before and after it under the same block ids:
// a table that reads back otherwise does so in both, and newMisread's filter of misreads before
// already held, which keys on the block id, sets it aside either way. Spanless, a render writes no
// more than the cells the tables hold, and its parse pads the rows a span leaves short on the
// read-back's own budget (ParseRendering). The fallback's tiers, which run only where after newly
// reads back otherwise and its text holds an `@`, read each tree they try as Render writes it, the
// rendering a write stores.
func FallBackMisreadWrite(before, after *Node, written func() (*Node, error)) (*Node, error) {
	tree, found, err := fallBackMisread(before, after, written, 0)
	if err := refuseMisread(found, nil, err); err != nil {
		return nil, err
	}
	return tree, nil
}

func fallBackMisread(before, after *Node, written func() (*Node, error), spanCells int) (*Node, misread, error) {
	stale := staleMisreadsOf(before, spanCells)
	read, readErr := readBackWritten(after, spanCells)
	if readErr != nil && !errors.Is(readErr, ErrSchema) {
		return after, misread{}, readErr
	}
	found, err := misreadSince(after, read.Tree, readErr, stale)
	if err != nil || found.reason == "" {
		return after, found, err
	}
	if !TextHoldsAt(after) {
		return after, found, nil
	}
	if spanCells != maxSpanCells {
		read, readErr = readBackWritten(after, maxSpanCells)
	}
	switch {
	case errors.Is(readErr, ErrSchema):
		return after, found, nil
	case readErr != nil:
		return after, misread{}, readErr
	}
	judge := misreadJudge(stale)
	done := judge
	if spanCells != maxSpanCells {
		done = func(next, _ *Node) (bool, error) {
			left, err := newMisread(stale, next, spanCells)
			return left.reason == "", err
		}
	}
	reading := func(*Node) (*Node, error) {
		tree, err := written()
		if err != nil {
			return nil, notRefusal(err)
		}
		return withReading(after, tree), nil
	}
	fallen, tier, _, err := fallBack(after, read, reading, nil, done, judge)
	if err != nil || tier == noFallback {
		return after, found, err
	}
	return fallen, misread{}, nil
}

func writtenAsBase(markdown string, doc *Node) (*Node, error) {
	base, err := parseWriteAsBase(markdown)
	if err != nil {
		return nil, notRefusal(err)
	}
	return withReading(doc, base), nil
}

func withReading(doc, reading *Node) *Node {
	inline := map[*Node][]*Node{}
	if !pairReadings(doc, reading, inline) {
		return nil
	}
	for textblock, nodes := range inline {
		carried, ok := carryUnwrittenMarks(textblock, nodes)
		switch {
		case !ok:
			return nil
		case inlineEqual(carried, textblock.Children):
			delete(inline, textblock)
		default:
			inline[textblock] = carried
		}
	}
	if len(inline) == 0 {
		return doc
	}
	return withInline(doc, inline)
}

func pairReadings(doc, reading *Node, inline map[*Node][]*Node) bool {
	if doc.Type != reading.Type {
		return false
	}
	if isTextblock(doc.Type) {
		if !inlineEqual(doc.Children, reading.Children) {
			inline[doc] = reading.Children
		}
		return true
	}
	if len(doc.Children) != len(reading.Children) {
		return false
	}
	for index, child := range doc.Children {
		if !pairReadings(child, reading.Children[index], inline) {
			return false
		}
	}
	return true
}

func withBaseReading(doc, back, base *Node) *Node {
	var triples []textblockReadings
	if !pairTextblocks(doc, back, base, &triples) {
		return nil
	}
	inline := map[*Node][]*Node{}
	for _, triple := range triples {
		if !TextHoldsAt(triple.tree) {
			continue
		}
		written := asWritten(triple.tree).Children
		if inlineEqual(written, triple.back.Children) || inlineEqual(written, triple.base.Children) {
			continue
		}
		if !inlineEqual(withoutLinks(written), withoutLinks(triple.base.Children)) {
			return nil
		}
		carried, ok := carryUnwrittenMarks(triple.tree, triple.base.Children)
		if !ok {
			return nil
		}
		inline[triple.tree] = carried
	}
	if len(inline) == 0 {
		return doc
	}
	return withInline(doc, inline)
}

func differsInLinksAlone(doc, tree *Node) bool {
	if doc == tree {
		return true
	}
	if doc.Type != tree.Type || doc.Text != tree.Text || !attrsEqualButBlockID(doc.Attrs, tree.Attrs) || !marksEqual(sortedMarks(doc.Marks), sortedMarks(tree.Marks)) {
		return false
	}
	if isTextblock(doc.Type) {
		return inlineEqual(withoutLinks(asWritten(doc).Children), withoutLinks(asWritten(tree).Children))
	}
	if len(doc.Children) != len(tree.Children) {
		return false
	}
	for index, child := range doc.Children {
		if !differsInLinksAlone(child, tree.Children[index]) {
			return false
		}
	}
	return true
}

func carryUnwrittenMarks(textblock *Node, reading []*Node) (carried []*Node, ok bool) {
	tree := textblock.Children
	if !holdsUnwrittenMark(tree) {
		return reading, true
	}
	if !inlineEqual(withoutLinks(asWritten(textblock).Children), withoutLinks(asWritten(&Node{Type: textblock.Type, Children: reading}).Children)) {
		return nil, false
	}
	for t, r := 0, 0; ; {
		tEnd, rEnd := textRunEnd(tree, t), textRunEnd(reading, r)
		run, ok := carryRun(tree[t:tEnd], reading[r:rEnd])
		if !ok {
			return nil, false
		}
		carried = append(carried, run...)
		ended := tEnd == len(tree)
		if ended != (rEnd == len(reading)) {
			return nil, false
		}
		if ended {
			return carried, true
		}
		leaf, other := tree[tEnd], reading[rEnd]
		if leaf.Type != other.Type {
			return nil, false
		}
		carried = append(carried, &Node{Type: other.Type, Attrs: other.Attrs, Text: other.Text, Marks: withAnchorsOf(leaf, other), Children: other.Children})
		t, r = tEnd+1, rEnd+1
	}
}

func carryRun(tree, reading []*Node) (run []*Node, ok bool) {
	text := stretchText(reading)
	if stretchText(tree) != text {
		return nil, false
	}
	treeCursor, readCursor := textCursor{nodes: tree, index: -1}, textCursor{nodes: reading, index: -1}
	carried := textRun{text: text}
	for start := 0; start < len(text); {
		anchored, read := treeCursor.at(start), readCursor.at(start)
		end := min(treeCursor.end, readCursor.end)
		carried.add(read.Attrs, start, end, withAnchorsOf(anchored, read))
		start = end
	}
	return carried.nodes, true
}

type textRun struct {
	text  string
	nodes []*Node
	from  int
}

func (r *textRun) add(attrs Attrs, start, end int, marks []Mark) {
	if last := len(r.nodes) - 1; last >= 0 && marksEqual(r.nodes[last].Marks, marks) {
		r.nodes[last].Text = r.text[r.from:end]
		return
	}
	r.from = start
	r.nodes = append(r.nodes, &Node{Type: "text", Attrs: attrs, Text: r.text[start:end], Marks: marks})
}

func withAnchorsOf(anchored, read *Node) []Mark {
	marks := make([]Mark, 0, len(read.Marks)+len(anchored.Marks))
	for _, mark := range read.Marks {
		if renderedMarkTypes[mark.Type] {
			marks = append(marks, mark)
		}
	}
	for _, mark := range anchored.Marks {
		if !renderedMarkTypes[mark.Type] {
			marks = append(marks, mark)
		}
	}
	sortMarks(marks)
	return marks
}

func withoutLinks(nodes []*Node) []*Node {
	out := make([]*Node, 0, len(nodes))
	for _, node := range nodes {
		marks := withoutMark(sortedMarks(node.Marks), "link")
		if last := len(out) - 1; node.Type == "text" && last >= 0 && out[last].Type == "text" && marksEqual(out[last].Marks, marks) {
			out[last] = &Node{Type: "text", Attrs: out[last].Attrs, Text: out[last].Text + node.Text, Marks: marks}
			continue
		}
		out = append(out, &Node{Type: node.Type, Attrs: node.Attrs, Text: node.Text, Marks: marks, Children: node.Children})
	}
	return out
}

// TextHoldsAt reports whether a text node at or under node holds an `@`. A reader links an email
// address only from text, and every address holds an `@`, so the write path's fallback leaves a
// tree whose text holds none as it is (FallBackEmailLinks), and a caller asks this before it
// renders such a tree for the fallback.
func TextHoldsAt(node *Node) bool {
	held := false
	Walk(node, func(child *Node) bool {
		held = child.Type == "text" && strings.IndexByte(child.Text, '@') >= 0
		return !held
	})
	return held
}

func holdsUnwrittenMark(nodes []*Node) bool {
	for _, node := range nodes {
		for _, mark := range node.Marks {
			if !renderedMarkTypes[mark.Type] {
				return true
			}
		}
		if holdsUnwrittenMark(node.Children) {
			return true
		}
	}
	return false
}

func readBackEither(tree, back, base *Node) *Node {
	var triples []textblockReadings
	if !pairTextblocks(tree, back, base, &triples) {
		return back
	}
	inline := map[*Node][]*Node{}
	for _, triple := range triples {
		written := asWritten(triple.tree).Children
		if !inlineEqual(written, triple.back.Children) && inlineEqual(written, triple.base.Children) {
			inline[triple.back] = triple.base.Children
		}
	}
	if len(inline) == 0 {
		return back
	}
	return withInline(back, inline)
}

func withBaseLinks(tree, back, base *Node) (*Node, bool) {
	var triples []textblockReadings
	if !pairTextblocks(tree, back, base, &triples) {
		return nil, false
	}
	inline := map[*Node][]*Node{}
	for _, triple := range triples {
		if inlineEqual(asWritten(triple.tree).Children, triple.back.Children) {
			continue
		}
		children, changed, aligned := baseLinksInline(triple.tree.Children, triple.back.Children, triple.base.Children)
		if aligned && changed {
			inline[triple.tree] = children
		}
	}
	if len(inline) == 0 {
		return nil, false
	}
	return withInline(tree, inline), true
}

type textblockReadings struct{ tree, back, base *Node }

func pairTextblocks(tree, back, base *Node, triples *[]textblockReadings) bool {
	if tree.Type != back.Type || tree.Type != base.Type {
		return false
	}
	if isTextblock(tree.Type) {
		*triples = append(*triples, textblockReadings{tree, back, base})
		return true
	}
	written := writtenChildren(tree)
	if len(written) != len(back.Children) || len(written) != len(base.Children) {
		return false
	}
	for index, child := range written {
		if !pairTextblocks(child, back.Children[index], base.Children[index], triples) {
			return false
		}
	}
	return true
}

func baseLinksInline(tree, back, base []*Node) (children []*Node, changed, aligned bool) {
	for t, b, g := 0, 0, 0; ; {
		tEnd, bEnd, gEnd := textRunEnd(tree, t), textRunEnd(back, b), textRunEnd(base, g)
		run, runChanged, ok := baseLinksRun(tree[t:tEnd], back[b:bEnd], base[g:gEnd])
		if !ok {
			return nil, false, false
		}
		if runChanged && !changed {
			changed = true
			children = slices.Clone(tree[:t])
		}
		switch {
		case runChanged:
			children = append(children, run...)
		case changed:
			children = append(children, tree[t:tEnd]...)
		}
		ended := tEnd == len(tree)
		if ended != (bEnd == len(back)) || ended != (gEnd == len(base)) {
			return nil, false, false
		}
		if ended {
			return children, changed, true
		}
		if tree[tEnd].Type != back[bEnd].Type || tree[tEnd].Type != base[gEnd].Type {
			return nil, false, false
		}
		if changed {
			children = append(children, tree[tEnd])
		}
		t, b, g = tEnd+1, bEnd+1, gEnd+1
	}
}

func textRunEnd(nodes []*Node, index int) int {
	for index < len(nodes) && nodes[index].Type == "text" {
		index++
	}
	return index
}

func stretchText(nodes []*Node) string {
	if len(nodes) == 1 {
		return nodes[0].Text
	}
	var text strings.Builder
	for _, node := range nodes {
		text.WriteString(node.Text)
	}
	return text.String()
}

type runAlignment struct {
	prefix, suffix, treeLen, readLen int
}

func alignRun(tree, read string) runAlignment {
	prefix := 0
	for prefix < len(tree) && prefix < len(read) && tree[prefix] == read[prefix] {
		prefix++
	}
	for prefix > 0 && (prefix < len(tree) && !utf8.RuneStart(tree[prefix]) || prefix < len(read) && !utf8.RuneStart(read[prefix])) {
		prefix--
	}
	suffix := 0
	for suffix < len(tree)-prefix && suffix < len(read)-prefix && tree[len(tree)-1-suffix] == read[len(read)-1-suffix] {
		suffix++
	}
	for suffix > 0 && !utf8.RuneStart(tree[len(tree)-suffix]) {
		suffix--
	}
	return runAlignment{prefix: prefix, suffix: suffix, treeLen: len(tree), readLen: len(read)}
}

func (a runAlignment) treeOffset(start int) int {
	switch {
	case start < a.prefix:
		return start
	case start >= a.readLen-a.suffix:
		return start - a.readLen + a.treeLen
	}
	return -1
}

func (a runAlignment) treeEnd(end int) int {
	switch {
	case end <= a.prefix:
		return end
	case end >= a.readLen-a.suffix:
		return end - a.readLen + a.treeLen
	}
	return -1
}

type linkPiece struct {
	start, end int
	tree       *Node
	treeStart  int
	links      [3]*Mark
}

const (
	treeLink = iota
	backLink
	baseLink
)

func (piece linkPiece) misread() bool {
	tree, back, base := piece.links[treeLink], piece.links[backLink], piece.links[baseLink]
	return !sameLink(back, base) || piece.tree != nil && !sameLink(tree, back) && (isEmailLink(tree) || isEmailLink(back))
}

func baseLinksRun(tree, back, base []*Node) (run []*Node, changed, ok bool) {
	text := stretchText(back)
	if stretchText(base) != text {
		return nil, false, false
	}
	treeText := stretchText(tree)
	align := alignRun(treeText, text)
	pieces := linkPieces(align, tree, back, base)
	if !slices.ContainsFunc(pieces, linkPiece.misread) {
		return nil, false, true
	}
	region := make([]bool, len(pieces))
	for _, group := range linkGroups(pieces) {
		if !slices.ContainsFunc(pieces[group[0]:group[1]], linkPiece.misread) {
			continue
		}
		for index := group[0]; index < group[1]; index++ {
			if pieces[index].tree == nil {
				return nil, false, false
			}
			region[index] = true
			changed = changed || !sameLink(pieces[index].links[treeLink], pieces[index].links[baseLink])
		}
	}
	if !changed {
		return nil, false, true
	}
	out := textRun{text: treeText}
	middleAdded := false
	middle := func() {
		if middleAdded {
			return
		}
		middleAdded = true
		start, end := align.prefix, align.treeLen-align.suffix
		offset := 0
		for _, node := range tree {
			nodeEnd := offset + len(node.Text)
			if nodeEnd > start && offset < end {
				out.add(node.Attrs, max(offset, start), min(nodeEnd, end), node.Marks)
			}
			offset = nodeEnd
		}
	}
	for index, piece := range pieces {
		if piece.tree == nil || piece.start >= align.readLen-align.suffix {
			middle()
		}
		if piece.tree == nil {
			continue
		}
		marks := piece.tree.Marks
		if region[index] {
			marks = withoutMark(slices.Clone(marks), "link")
			if link := piece.links[baseLink]; link != nil {
				marks = append(marks, *link)
			}
			sortMarks(marks)
		}
		out.add(piece.tree.Attrs, piece.treeStart, piece.treeStart+piece.end-piece.start, marks)
	}
	middle()
	return out.nodes, true, true
}

func linkPieces(align runAlignment, tree, back, base []*Node) []linkPiece {
	cursors := [3]textCursor{{nodes: tree, index: -1}, {nodes: back, index: -1}, {nodes: base, index: -1}}
	middleEnd := align.readLen - align.suffix
	var pieces []linkPiece
	for start := 0; start < align.readLen; {
		piece := linkPiece{start: start, end: align.readLen, treeStart: -1}
		switch {
		case start < align.prefix:
			piece.end = align.prefix
		case start < middleEnd:
			piece.end = middleEnd
		}
		for reading := range cursors {
			offset := start
			if reading == treeLink {
				if offset = align.treeOffset(start); offset < 0 {
					continue
				}
			}
			node := cursors[reading].at(offset)
			piece.links[reading] = linkMarkOf(node)
			end := cursors[reading].end
			if reading == treeLink {
				piece.tree, piece.treeStart = node, offset
				if start >= align.prefix {
					end += align.readLen - align.treeLen
				}
			}
			piece.end = min(piece.end, end)
		}
		pieces = append(pieces, piece)
		start = piece.end
	}
	return pieces
}

type textCursor struct {
	nodes      []*Node
	index, end int
}

func (c *textCursor) at(offset int) *Node {
	for c.end <= offset {
		c.index++
		c.end += len(c.nodes[c.index].Text)
	}
	return c.nodes[c.index]
}

func linkGroups(pieces []linkPiece) [][2]int {
	var spans [][2]int
	for reading := range 3 {
		for start := 0; start < len(pieces); {
			link := pieces[start].links[reading]
			end := start + 1
			for link != nil && end < len(pieces) && sameLink(link, pieces[end].links[reading]) {
				end++
			}
			if link != nil {
				spans = append(spans, [2]int{start, end})
			}
			start = end
		}
	}
	slices.SortFunc(spans, func(a, b [2]int) int { return cmp.Compare(a[0], b[0]) })
	var groups [][2]int
	for _, span := range spans {
		if last := len(groups) - 1; last >= 0 && span[0] < groups[last][1] {
			groups[last][1] = max(groups[last][1], span[1])
			continue
		}
		groups = append(groups, span)
	}
	return groups
}

func linkMarkOf(node *Node) *Mark {
	for index := range node.Marks {
		if node.Marks[index].Type == "link" {
			return &node.Marks[index]
		}
	}
	return nil
}

func sameLink(a, b *Mark) bool {
	if a == nil || b == nil {
		return a == b
	}
	return markAttrsEqual(a.Attrs, b.Attrs)
}

func isEmailLink(link *Mark) bool {
	if link == nil {
		return false
	}
	return mailtoHref(attrsOf[LinkAttrs](link.Attrs.Core).Href.Value())
}

func withInline(node *Node, inline map[*Node][]*Node) *Node {
	if children, ok := inline[node]; ok {
		return &Node{Type: node.Type, Attrs: node.Attrs, Text: node.Text, Marks: node.Marks, Children: children}
	}
	if isTextblock(node.Type) {
		return node
	}
	var children []*Node
	for index, child := range node.Children {
		next := withInline(child, inline)
		if next != child && children == nil {
			children = slices.Clone(node.Children)
		}
		if children != nil {
			children[index] = next
		}
	}
	if children == nil {
		return node
	}
	return &Node{Type: node.Type, Attrs: node.Attrs, Text: node.Text, Marks: node.Marks, Children: children}
}
