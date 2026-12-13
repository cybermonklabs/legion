package pmdoc

import (
	"cmp"
	"errors"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"
)

// maxEmailFallbackRounds bounds how many times the fallback's first tier (baseLinksTier) gives a
// tree the base's links and reads the result back. Each round renders the tree and parses the
// rendering twice. Every tree the tier is known to change reads back after one round
// (TestLinkifyStoresEveryClassicSeedShape), so a tree still misread after this many goes on to the
// next tier.
const maxEmailFallbackRounds = 4

// fallbackTier is where the write path's fallback (R4 of INFRA-4224) found the tree a write
// stores, its tiers tried in this order where a tree's rendering reads back otherwise, whatever
// the misread's cause (a link, emphasis beside it, a web address). The base reader is GFM's links
// with Dispatch's rule for the whole address (wholeEmailLinks) not applied (baseEmailReader), how
// an address was read before that rule.
type fallbackTier int

const (
	// noFallback: the tree reads back as written, or no tier gives a tree the write stores.
	noFallback fallbackTier = iota
	// baseLinksTier: the tree with the base reader's links where the rule's and the base's
	// readings of its rendering hold different links, or the tree and the rule's reading do with
	// one of them an email link, in each textblock that reads back otherwise (withBaseLinks),
	// which reads back as written.
	baseLinksTier
	// baseReadingTier: the base reader's whole reading of the text, which reads back as written:
	// on a write whose markdown is known (ParseWritten) that markdown read by the base reader with
	// the block ids its parse for the write gives (writtenAsBase), and on the live path the tree's
	// rendering read by the base reader (withBaseReading).
	baseReadingTier
	// baseStoredTier: that reading as the base stores it, rendered as the build before the rule
	// wrote it where no spelling reads back under the rule (inlineWithEscapes): its rendering reads
	// back as written, each textblock the rule reads otherwise read by the base reader
	// (readBackEither). It is the one stored rendering that does not read back as itself under the
	// rule, since refusing a text the base stores is the larger fault.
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

// fallBackEmailLinksRead is FallBackEmailLinks of doc, whose rendering read reads back as it
// does, otherwise or not.
func fallBackEmailLinksRead(doc *Node, read WrittenReadBack) (*Node, bool, error) {
	tree, _, err := fallBackLive(doc, read)
	return tree, tree != doc, err
}

// fallBackLive is FallBackEmailLinks of doc, whose rendering read reads back as it does, with the
// tier that gave the tree answered: the live path's fallback, whose tree the settlement writes into
// a live room and versions (R1 of INFRA-4848, the browser path's rule). It judges each tree it
// tries by what that tree changes in doc (misreadSince over doc's own misreads, as NewMisread
// judges a write), not by whether the whole document reads back: a block doc already reads back
// otherwise, the same way under the same block id, stops no repair, so neither an attribute no
// rendering writes (a heading's `id`, a list item's label and list type) nor a typed list item's
// `spread` elsewhere in the document stops one, and each block the tree changes reads back. It
// adds no link on a run R1's rule, reading doc's rendering, links whole (liveKeep): the browser
// editor links such an address itself once the person ends it, so the settlement writes no link
// into an address a person may still be typing, and the version, doc's rendering, reads it as one
// whole link. It still adds a link a pasted shape needs where the renderer cannot write the rule's
// tree, which the rule does not link whole, or does not read back once the tier's other links are
// written. A tier whose tree is doc once those links are off gives no tree.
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

// readTextblocks maps each textblock of tree to the textblock back, what tree's rendering reads
// back as, holds in its place, where the two pair block for block (pairTextblocks), and is empty
// where they do not.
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

// liveKeep is the live path's keep (fallBack) for doc, the room's tree, whose rendering reads back
// as read, which backs pairs textblock by textblock.
type liveKeep struct {
	doc   *Node
	read  WrittenReadBack
	backs map[*Node]*Node
}

// keep is tree, a tier's tree of doc, with each link the tier adds on text doc holds with no link
// taken off where R1's rule links that run whole (EmailLink.Whole), reading the textblock as Go
// reads doc's rendering (emailLinksRead over backs, or EmailLinksInText of a textblock backs pairs
// with none), and reading it so in the tree left too, or where the textblock left reads back as
// itself (inlineEqual): a phantom link that only doc's failed first writing (`ats: false`) made
// stays off because the textblock without it reads back as written, while a link the reader would
// neither link nor read back cleanly once the tier's other links are written stays. Only the
// textblocks tree changed are read. It answers the tree left with the read-back of its rendering;
// tree itself, and no read-back, where no link comes off; and doc where the tier changes nothing
// else. err is an error reading the tree left back that is no refusal; a refused read-back takes
// no link off.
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

// wholeDrops is each textblock of doc that tree changes mapped to the links tree adds on text doc
// holds with no link that R1's rule links whole on doc's textblock (emailLinksRead over backs, or
// EmailLinksInText where backs pairs the textblock with none).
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

// withoutDrops is tree with each link drops names taken off, or doc where no textblock then
// differs from doc.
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

// changedTextblocks calls visit with each textblock of doc that tree, a tier's tree of doc, which
// holds doc's blocks one for one, holds as another node, and that node. A node the two share is
// not walked.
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

// wholeLinksAdded is each of links, the email links R1's rule makes in room's text, a textblock of
// the live document, that is whole (EmailLink.Whole) and that repaired, a tier's reading of room,
// holds as one link to the same address on exactly that text, which room holds with no link. It is
// none where the two hold other text.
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

// eachLinkRun calls visit with each longest run of nodes, a textblock's inline nodes, under one
// link: its offsets in their inline text (inlineText), its href and its nodes.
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

// withoutLinksOver is nodes, a textblock's inline nodes, with the link taken off each run of them
// under one link that drop names by its offsets and href, neighbouring text nodes under the same
// marks then one, as the parser joins them. It is nodes itself where drop is empty; no node is
// written.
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

// appendJoined is nodes with node after them, joined into the last where both are text under the
// same marks, as the parser joins them; no node is written.
func appendJoined(nodes []*Node, node *Node) []*Node {
	if last := len(nodes) - 1; node.Type == "text" && last >= 0 && nodes[last].Type == "text" && marksEqual(sortedMarks(nodes[last].Marks), sortedMarks(node.Marks)) {
		joined := *nodes[last]
		joined.Text += node.Text
		nodes[last] = &joined
		return nodes
	}
	return append(nodes, node)
}

// inlineLength is how much of a textblock's inline text (inlineText) node stands for.
func inlineLength(node *Node) int {
	if node.Type == "text" {
		return len(node.Text)
	}
	return len(objectReplacement)
}

// readsBackJudge takes a tree of the fallback where back, what its rendering reads back as, is the
// tree as written: the read-back itself for a tree of the first two tiers, and for the third
// tier's that read-back with each textblock the rule reads otherwise read by the base reader
// (readBackEither).
func readsBackJudge(next, back *Node) (bool, error) {
	return readsBackAsWritten(next, back), nil
}

// misreadJudge takes a tree of the fallback where back, what its rendering reads back as, holds no
// misread but those stale holds already (misreadSince): the judge of a path that judges each tree
// by what it changes in the document stale is of (fallBackLive, fallBackMisread).
func misreadJudge(stale func() (staleMisreads, error)) func(next, back *Node) (bool, error) {
	return func(next, back *Node) (bool, error) {
		left, err := misreadSince(next, back, nil, stale)
		return left.reason == "", err
	}
}

// fallBack is the write path's fallback for doc, whose rendering read reads back otherwise: the
// tree of the first tier (fallbackTier) that gives one a write stores, that tier, and the tree's
// read-back, or doc, noFallback and read where no tier does. reading is the second tier's tree,
// given the base's reading of doc's rendering, or nil where there is none; it is asked only where
// the first tier gives no tree. done judges a tree of the first two tiers by its read-back;
// stored judges the third tier's by its rendering's read-back with each textblock the rule reads
// otherwise read by the base reader (readBackEither). The third tier's tree is reading, or doc
// where reading is doc. err is reading's error or any other error but a refusal (ErrSchema), which
// is this package's bug; a refused step ends its tier.
//
// A tier's tree is taken only where it differs from doc in its links alone (differsInLinksAlone),
// and otherwise the next tier is tried, or the write refused (R1 of INFRA-4848): the base reader's
// reading of a text the base refuses can read emphasis beside an address otherwise than the rule
// does, `_$}@e.co_` beside bold as `*$}@e.co*` with its delimiters as text, and a write that
// stored that reading would store text or marks no one wrote.
//
// keep is the part of a tier's tree the path stores (the live path's liveKeep), with the read-back
// of its rendering where keep read it back, or nil where the path stores each tier's tree whole.
// Where keep leaves doc of the first tier's tree, that tier gives no tree; where it leaves doc of
// the second tier's, done is not asked, and the third tier judges that tier's whole tree against
// doc's own read-back, answering doc where stored takes it. Otherwise what keep leaves is what the
// tier answers, judged by done and stored as the tier's whole tree, or as what keep leaves where
// that reads back as itself, against the read-back of what keep leaves: so it reads back as the
// tier's tree, the reader putting back the links keep took off, or as itself without phantom links
// that only doc's failed first writing (`ats: false`) made.
//
// A reader links an address only from text holding an `@`, so where doc's text holds none
// (TextHoldsAt) every reading of the base is the rule's, and no tier is tried: a tree of the base
// there would only be the misread itself.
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
		// Drop any link added on a run R1's rule links whole on doc's textblock before the repair
		// when the tree without those links reads back as itself: a trailing-underscore run such
		// as `y@z.co_` that neither the rule nor main links is only linked in read.Tree because
		// another misread in the textblock kept the renderer on its `ats: false` first writing.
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

// notRefusal is err where it is no refusal (ErrSchema), and nil where it is one.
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

// fallBackMisread is FallBackMisread reading before and each tree back with their tables' spans
// adding at most spanCells empty cells, as newMisread does. before is read back once, for after
// and every tree a tier tries (staleMisreadsOf). Where spanCells is maxSpanCells, after is read
// back once, for its own judging and for the tiers, and a tree of the first two tiers is judged by
// the read-back the tier made of it; spanless, after is read back again as Render writes it for
// the tiers, and each tree is read back again as newMisread reads it. A refusal of written's
// reading leaves no second tier.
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

// writtenAsBase is markdown, a write's, read by the base reader (parseWriteAsBase), with the block
// ids and attributes doc, the write's parse of the same markdown (parseForWrite), gives its
// blocks (withReading), or nil where the base reader refuses the markdown or reads other blocks.
// It is the second tier's tree of a write whose markdown is known (baseReadingTier).
func writtenAsBase(markdown string, doc *Node) (*Node, error) {
	base, err := parseWriteAsBase(markdown)
	if err != nil {
		return nil, notRefusal(err)
	}
	return withReading(doc, base), nil
}

// withReading is doc with each textblock whose inline nodes reading, another reader's tree of the
// same text, holds otherwise holding reading's, each mark doc's textblock holds that the rendering
// does not write laid over the same text there (carryUnwrittenMarks): doc itself where no
// textblock changes, and nil where the two do not hold blocks of the same kinds one for one
// (pairReadings), or where a textblock whose marks are to be laid holds other text (the second
// tier then gives no tree, and the next is tried). Every block keeps doc's node, its id and every
// attribute.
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

// pairReadings adds to inline each textblock of doc whose inline nodes reading, another reader's
// tree of the same markdown, holds otherwise, mapped to reading's. It reports false where the two
// do not hold blocks of the same kinds, one for one.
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

// withBaseReading is the live path's second tier (baseReadingTier): doc, whose rendering reads
// back as back and as base under the base reader, with each textblock that reads back otherwise
// and whose text holds an `@` (TextHoldsAt) holding base's inline nodes, where they are not doc's
// as written already: in a textblock whose text holds none, base reads what the rule reads, the
// misread itself. Each mark the rendering does not write that such a textblock holds (an anchor),
// which base's reading has not, is laid over the same text there (carryUnwrittenMarks), so a
// person's anchored textblock is repaired too. Every block keeps doc's node, its id and every
// attribute. It is doc itself where no textblock changes, and nil where the three do not pair
// block for block (pairTextblocks), or where base reads a textblock to change otherwise than doc
// writes it in anything but its links (withoutLinks): base then misreads the textblock's text or
// marks too, as `_$}@e.co_` beside bold, read back as `*$}@e.co*` with its delimiters as text, and
// a write that stored that reading would store text or marks no one wrote, where the base refuses
// an edit writing them. So the tier changes only a textblock's links.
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

// differsInLinksAlone reports whether tree, a tier's tree of doc, holds doc's blocks, text, marks
// and attributes but for their block ids, so that the two differ in their links alone: they hold
// nodes of the same kinds one for one, and each textblock of the two, as written (asWritten) with
// no link mark (withoutLinks), holds the same inline nodes. A node the two share is not walked.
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

// carryUnwrittenMarks is reading, the inline nodes another reader reads textblock's text as, with
// each mark of textblock's that the rendering does not write (a comment's, a suggestion's or an
// ask's anchor; renderedMarkTypes) laid over the same text, and each mark of reading's the
// rendering does not write taken off, so the anchors are textblock's: each text of reading cut
// where an anchor of textblock's starts or ends (textCursor), and each inline node that is no text
// given the anchors of textblock's node in its place. Neighbouring texts under the same marks are
// one, as the parser joins them. It is reading itself where textblock holds no such mark, and ok
// is false where the two, as written with no link mark (asWritten, withoutLinks), hold other text
// or other inline nodes: there is no same text to lay an anchor over.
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

// carryRun is reading, a stretch of text nodes between two inline nodes that are not text, with the
// anchors of tree, the stretch of the textblock that holds them, laid over the same text
// (carryUnwrittenMarks); ok is false where the two stretches hold other text.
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

// textRun is a stretch of text nodes over text, built piece by piece (add) as carryRun and
// baseLinksRun build theirs: a piece under the same marks as the node last added extends that
// node, as the parser joins them. from is where the node last added starts in text.
type textRun struct {
	text  string
	nodes []*Node
	from  int
}

// add adds the piece of text from start to end under marks, a node of its own with attrs where
// the node last added holds other marks.
func (r *textRun) add(attrs Attrs, start, end int, marks []Mark) {
	if last := len(r.nodes) - 1; last >= 0 && marksEqual(r.nodes[last].Marks, marks) {
		r.nodes[last].Text = r.text[r.from:end]
		return
	}
	r.from = start
	r.nodes = append(r.nodes, &Node{Type: "text", Attrs: attrs, Text: r.text[start:end], Marks: marks})
}

// withAnchorsOf is the marks of read with each mark the rendering does not write taken off and
// anchored's put on in their place (renderedMarkTypes), in order (sortMarks).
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

// withoutLinks is nodes, a textblock's inline nodes, with no link mark: each node without its
// link, its other marks in order (sortedMarks), and neighbouring text nodes under the same marks
// joined, as the parser joins them. nodes is not written.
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

// holdsUnwrittenMark reports whether a node among nodes, or under one, holds a mark the rendering
// does not write (renderedMarkTypes).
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

// readBackEither is back, what tree's rendering reads back as, with each textblock that reads
// back otherwise than tree writes it holding base's inline nodes, base being the base reader's
// reading of the same rendering, where base reads it as tree writes it: the reading the third
// tier (baseStoredTier) holds its tree to. It is back where the three do not pair block for block.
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

// withBaseLinks is the first tier (baseLinksTier): tree with the base's links where back, tree's
// read-back, and base, the base reader's reading of the same rendering, read them otherwise,
// in each textblock that reads back otherwise than tree writes it (baseLinksInline). ok is false
// where the three do not pair block for block (as misreads pairs a block with its read-back,
// writtenChildren) or where no text takes a link it did not hold; a textblock whose inline nodes
// do not align keeps its own. Only the textblocks it changes, and the blocks above them, are
// copies.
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

// textblockReadings is one textblock of a tree, the one it reads back as, and the one the base
// reads in the same rendering.
type textblockReadings struct{ tree, back, base *Node }

// pairTextblocks adds to triples each textblock under tree with the textblock of back and of base
// it pairs with, back and base being two readings of tree's rendering: tree's written children
// (writtenChildren) pair one to one with each reading's children, of the same kinds. It reports
// false where they do not.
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

// baseLinksInline is tree, a textblock's inline nodes, with the base's links where back reads
// them otherwise (baseLinksRun), base and back being two readings of its rendering, and whether
// that changed a link. Each stretch of text nodes is taken with the stretches of the other two
// between the same inline nodes; aligned is false where the three do not hold inline nodes of the
// same kinds in the same order, or where a link to take reaches text the tree holds otherwise
// than the readings do.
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

// textRunEnd is the index of the first node of nodes from index on that is no text node, or
// len(nodes).
func textRunEnd(nodes []*Node, index int) int {
	for index < len(nodes) && nodes[index].Type == "text" {
		index++
	}
	return index
}

// stretchText is the text of a stretch of text nodes, written whole.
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

// runAlignment places a run's text as the tree holds it against the text both readings of its
// rendering hold there, which may differ where the rendering reads back otherwise (`)` under
// emphasis read back as `*)*`): the two agree on their first prefix bytes and their last suffix
// bytes, each cut at a character's start, and the middle between is the tree's own, which no
// offset of the readings' maps to. treeLen and readLen are the two texts' lengths.
type runAlignment struct {
	prefix, suffix, treeLen, readLen int
}

// alignRun is the runAlignment of tree, a run's text, with read, the readings' text there.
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

// treeOffset is the tree's offset where a piece starting at start in the readings' text starts,
// or -1 for a piece inside the middle: a piece at the end of the prefix starts the suffix where
// no middle of the readings' stands between them.
func (a runAlignment) treeOffset(start int) int {
	switch {
	case start < a.prefix:
		return start
	case start >= a.readLen-a.suffix:
		return start - a.readLen + a.treeLen
	}
	return -1
}

// treeEnd is the tree's offset where a piece ending at end in the readings' text ends, or -1 for
// a piece ending inside the middle.
func (a runAlignment) treeEnd(end int) int {
	switch {
	case end <= a.prefix:
		return end
	case end >= a.readLen-a.suffix:
		return end - a.readLen + a.treeLen
	}
	return -1
}

// linkPiece is a stretch of a run's text, from start to end in the readings' text, over which
// each reading holds one text node: tree is the tree's, at treeStart in the tree's text, or nil
// inside the middle (runAlignment), and links the link each reading holds there, or nil, in the
// order treeLink, backLink and baseLink name.
type linkPiece struct {
	start, end int
	tree       *Node
	treeStart  int
	links      [3]*Mark
}

// The readings of a linkPiece's links: the tree's, its read-back's and the base's.
const (
	treeLink = iota
	backLink
	baseLink
)

// misread reports whether the piece holds a link the base reads otherwise than the read-back
// does, or the tree and its read-back hold different links there, one of them an email link.
func (piece linkPiece) misread() bool {
	tree, back, base := piece.links[treeLink], piece.links[backLink], piece.links[baseLink]
	return !sameLink(back, base) || piece.tree != nil && !sameLink(tree, back) && (isEmailLink(tree) || isEmailLink(back))
}

// baseLinksRun is tree, a stretch of text nodes between two inline nodes that are not text, with
// the base's links where back reads them otherwise, and whether that changed a link; ok is false
// where back's and base's stretches hold other text, or where a link to take reaches the middle
// of the tree's text (runAlignment). The text that takes base's links is each piece where back and
// base hold different links, or tree and back do with one of them an email link
// (linkPiece.misread), and every link of tree, back or base that reaches into it, and every link
// that reaches into those: every piece of each group of overlapping links (linkGroups) that holds
// such a piece. There a node keeps tree's other marks and attributes and holds base's link, or
// none where base holds none. Neighbouring nodes under the same marks are one, as the parser
// joins them.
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
	// middle adds the tree's own nodes over the middle of its text, once.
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

// linkPieces cuts the readings' text of a run, which back and base each hold as a stretch of text
// nodes and tree holds as align places it, wherever a node of any of them ends and where the
// middle starts and ends (linkPiece).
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
				// The tree's node ends at end in the tree's text: in the prefix that is the
				// readings' offset too, and a node reaching past the prefix leaves the piece
				// ending there; in the suffix the readings' offset is that moved by the
				// difference of the two texts' lengths.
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

// textCursor walks a stretch of text nodes by offset into their text: index is the node holding
// the last offset asked for, and end where that node's text ends.
type textCursor struct {
	nodes      []*Node
	index, end int
}

// at is the node whose text holds offset, which no earlier question passed.
func (c *textCursor) at(offset int) *Node {
	for c.end <= offset {
		c.index++
		c.end += len(c.nodes[c.index].Text)
	}
	return c.nodes[c.index]
}

// linkGroups is each group of pieces the links of the three readings overlap into, as [start,
// end) indexes into pieces in order: a link is each longest run of pieces one reading holds under
// one link, and two links that share a piece share a group.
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

// linkMarkOf is node's link mark, or nil where it holds none.
func linkMarkOf(node *Node) *Mark {
	for index := range node.Marks {
		if node.Marks[index].Type == "link" {
			return &node.Marks[index]
		}
	}
	return nil
}

// sameLink reports whether a and b, two link marks or nil, are one link: both none, or both to
// the same target under the same title.
func sameLink(a, b *Mark) bool {
	if a == nil || b == nil {
		return a == b
	}
	return markAttrsEqual(a.Attrs, b.Attrs)
}

// isEmailLink reports whether link is a link to a mailto: URL, its scheme in any case, as the email
// rule reads one (mailtoHref).
func isEmailLink(link *Mark) bool {
	if link == nil {
		return false
	}
	return mailtoHref(attrsOf[LinkAttrs](link.Attrs.Core).Href.Value())
}

// withInline is node with each textblock inline names holding the inline nodes it maps to: a copy
// of each such textblock and of every block above one, and node's own nodes everywhere else.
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
