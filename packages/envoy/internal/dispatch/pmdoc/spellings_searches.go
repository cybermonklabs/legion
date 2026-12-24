package pmdoc

import (
	"errors"
	"maps"
	"slices"
)

// A write's renders that search (renderDocument's speller, the rungs a render as given writes at,
// the nearest losses, the read-backs) run through its Spellings, each within the place of the form
// the write passes: the memo answers a search it keeps, a lookup-only view answers one it lacks
// with *NeedsSpelling and searches nothing, and otherwise the search runs within the place and is
// kept. Each such search stops at its work bound (WorkBound) and at the place's deadline, and in a
// search the stop cut short, a block holding a node at its nearest spelling is not judged by a
// read-back (searcher.cut): the write's spelling stores it with that loss. Where no stop cuts a
// search, each method answers what the function of its name answers, bytes and verdicts alike.

// searcher makes a render's searches through s within form's place. A nil searcher makes them as
// the functions without Spellings do, with no place and no bound.
type searcher struct {
	s    *Spellings
	form Form
}

func (s *Spellings) searcher(form Form) *searcher {
	return &searcher{s: s, form: form}
}

// reads is the memo q reads renderings through (writeMemo.read), nil for a nil searcher.
func (q *searcher) reads() *writeMemo {
	if q == nil {
		return nil
	}
	return q.s.shared()
}

// searchedRender is one search a write's Spellings keeps: a copy of the tree it searched, the cells
// its tables' spans may add, the documentSpeller settled on that copy, which no settle writes in,
// and the ids of every block in a top-level block that is the stop's (cut, cutBlocks), nil where no
// stop cut it short. left says a spelling left it (spellBudget.leaveSettle) and no search has taken
// it yet; lent, that its speller's blocks still read the tree that spelling settled, not the copy.
type searchedRender struct {
	tree      *Node
	spanCells int
	speller   *documentSpeller
	cut       map[string]bool
	left      bool
	lent      *lentTree
}

// lentTree is the tree a spelling settled, which the settle it left (spellBudget.leaveSettle)
// still reads, and that tree's top-level blocks as they stood at the leave. Its caller may change
// it in place after, or put another block at a place and change the one it took out.
type lentTree struct {
	root   *Node
	blocks []*Node
}

// unchanged reports whether the lent tree still holds the blocks it held at the leave and equals
// key, the copy made then: the settle stands for its content only while both hold.
func (l *lentTree) unchanged(key *Node) bool {
	return slices.Equal(l.root.Children, l.blocks) && spellsAlike(key, l.root)
}

// settled is the search of a render of doc, its tables' spans adding at most spanCells cells: the
// one q's memo keeps of an equal tree (spellsAlike), or *NeedsSpelling from a lookup-only view, or
// the search made within q's place and kept. A lookup-only view takes no settle a spelling left
// that no search took yet, so the view answers as it did before the spelling left it, and the
// search that takes it is Fill's.
func (q *searcher) settled(doc *Node, spanCells int) (*searchedRender, error) {
	m := q.s.shared()
	if searched := m.searchedOf(doc, spanCells); searched != nil && !(searched.left && q.s.lookupOnly) {
		if searched.left {
			searched.left = false
			leftSettleReuses.Add(1)
		}
		return searched, nil
	}
	if q.s.lookupOnly {
		return nil, &NeedsSpelling{tree: cloneNode(doc), spanCells: spanCells}
	}
	tree := cloneNode(doc)
	speller, err := settledWithin(q.form.Place(), tree, spanCells)
	if err != nil {
		return nil, err
	}
	searched := &searchedRender{tree: tree, spanCells: spanCells, speller: speller, cut: cutBlocks(speller)}
	if searched.cut != nil {
		m.stopped++
	}
	m.searched = append(m.searched, searched)
	return searched, nil
}

// searchedOf is the search m keeps of a tree equal to doc, nil for none. A settle a spelling left
// whose lent tree changed since the leave stands for no tree, and is dropped.
func (m *writeMemo) searchedOf(doc *Node, spanCells int) *searchedRender {
	if m == nil {
		return nil
	}
	for index, searched := range m.searched {
		if searched.spanCells != spanCells || !spellsAlike(searched.tree, doc) {
			continue
		}
		if searched.lent != nil && !searched.lent.unchanged(searched.tree) {
			m.searched = slices.Delete(m.searched, index, index+1)
			return nil
		}
		return searched
	}
	return nil
}

// A spelling and a search of the same tree settle it alike (newDocumentSpellerIn, settle): the
// same speller of an equal tree, its tables' spans adding maxSpanCells cells, its layout recorded,
// in a budget each makes fresh in its place (newSpellBudget) whose work bound is measured on the
// first choice of its own tree (boundFrom, settledWithin and spellWithBudget), so each counts the
// same work at each check and stops at the same one. The two budgets part only at the place's
// deadline, where the search's stops (stopsAtDeadline) and the spelling's takes the hold path
// (atDeadline), and at the spelling's wait (SlowSpellingsForTest, waitIfSlowed), which the search
// makes none of. So a settle the work bound did not stop, made in the same place while its
// deadline has not passed and no wait is set, stands for the other's: a spelling takes a search's
// (settledBefore) and leaves its own for a search (leaveSettle) where the rendering it settled on
// fits the spelling's room, since the room's fit writes into the speller after the settle. A
// settle so taken finished earlier in the same place: a write whose second settle would have
// crossed the deadline stores what the first settled.

// settlesAlike reports whether u, a spelling's budget, still stands as the fresh budget it settles
// in, measuring its bound on its tree's first choice, sharing with a write's Spellings, with no wait
// set and its place's deadline not passed: a settle in it stands for one in a search's budget of
// the same place, and one in that budget for one in it, where neither stops.
func (u *spellBudget) settlesAlike() bool {
	return u.write != nil && u.bound == 0 && u.tree != nil && u.work == 0 && u.readings == 0 && !u.stopped &&
		!u.unread && !u.firstChoice && !u.hold && !u.stopsAtDeadline && !u.inexact && !u.measured &&
		(slowSpellings.Load() <= 0 || u.place == nil) && !u.pastDeadline()
}

// settledBefore is a copy of the settle searched made of tree, the search of an equal tree a
// write's Spellings keeps, standing for the settle a spelling in u, which stands fresh
// (settlesAlike), is about to make of tree within room (spellWithinRoom), u then counting what that
// settle would have left it counting (countedAs); nil where searched is nil or does not stand for
// it: made in another place, stopped, passing room, or left by another spelling on that spelling's
// own tree (lent), which this spelling's result would then share. The copy is the spelling's own,
// on tree and u, and shares with searched what no fit or reading of the spelling writes, since none
// runs a fit; its result tree shares the search's nodes, as a spelling given again shares the
// first's, which no write changes (Spellings).
func (u *spellBudget) settledBefore(searched *searchedRender, tree *Node, room int) *documentSpeller {
	if searched == nil || searched.lent != nil {
		return nil
	}
	settled := searched.speller
	if settled.budget.place != u.place || !settled.budget.deadline.Equal(u.deadline) || settled.budget.stopped || !fitsWithin(settled, room) {
		return nil
	}
	u.countedAs(settled.budget, tree)
	own := *settled
	own.doc, own.budget = tree, u
	settleReuses.Add(1)
	return &own
}

// countedAs puts on u what from counted settling a tree equal to tree, which a settle of tree in u
// would have counted (settlesAlike): u keeps its own place, deadline, path-wide check and write,
// stops at its deadline as it did, and waits where its wait was still to come and from read
// nothing. The blocks from saw first are those at the same places of tree (firstSeen).
func (u *spellBudget) countedAs(from *spellBudget, tree *Node) {
	counted := *from
	counted.spellGuard, counted.place, counted.deadline = u.spellGuard, u.place, u.deadline
	counted.write, counted.kept = u.write, u.kept
	counted.stopsAtDeadline = u.stopsAtDeadline
	counted.slowPending = u.slowPending && from.readings == 0
	counted.seen = maps.Clone(from.seen)
	if counted.tree != nil {
		counted.tree = tree
	}
	*u = counted
}

// leaveSettle keeps in the write's Spellings (u.write) a copy of s, the settle a spelling in u has
// just made, for a search of the same tree still to come (settled), where it stands for that
// search's own (settledWithin): the work bound did not stop it, the place's deadline has not
// passed, and its rendering fits room, so no fit writes into s. u stood fresh when s began
// (settlesAlike). The copy is keyed on the copy of the tree the spelling's Spellings keeps, and
// holds a budget of its own as the search's would stand: stopping at the deadline, with no wait,
// and each block counted in it, so nothing the spelling counts after changes what it answers. Its
// blocks still read s's tree, which it lends (lentTree) for as long as that tree stays unchanged.
func (u *spellBudget) leaveSettle(s *documentSpeller, room int) {
	if u.stopped || u.pastDeadline() || !fitsWithin(s, room) {
		return
	}
	var key *Node
	if u.kept != nil {
		key = u.kept.get()
	} else {
		key = cloneNode(s.doc)
	}
	left := *u
	left.stopsAtDeadline, left.slowPending, left.write, left.kept = true, false, nil, nil
	left.seen = maps.Clone(u.seen)
	if left.tree != nil {
		left.tree = key
	}
	copied := *s
	copied.doc, copied.budget = key, &left
	copied.blocks = make([]*blockSpeller, len(s.blocks))
	for index, b := range s.blocks {
		if b != nil {
			block := *b
			block.budget = &left
			copied.blocks[index] = &block
		}
	}
	lent := &lentTree{root: s.doc, blocks: slices.Clone(s.doc.Children)}
	u.write.searched = append(u.write.searched, &searchedRender{tree: key, spanCells: maxSpanCells, speller: &copied, left: true, lent: lent})
}

// cut is the ids of the blocks that are the stop's in q's search of doc (searchedRender.cut), nil
// for a nil searcher or where no stop cut that search short.
func (q *searcher) cut(doc *Node, spanCells int) map[string]bool {
	if q == nil || q.s.memo == nil || q.s.memo.stopped == 0 {
		return nil
	}
	if searched := q.s.memo.searchedOf(doc, spanCells); searched != nil {
		return searched.cut
	}
	return nil
}

// settledWithin is doc's documentSpeller settled within place, its layout recorded: its work bound
// is that of doc's first choice (WorkBound), and it stops there and at the place's deadline
// (stopsAtDeadline). Its first pass measures the first choice only where it writes tables with as
// many span cells as the first choice does.
func settledWithin(place Place, doc *Node, spanCells int) (s *documentSpeller, err error) {
	defer recoverPanic(&s, &err, "spelling a document")
	budget := newSpellBudget(place).boundFrom(doc)
	budget.stopsAtDeadline = true
	budget.inexact = spanCells != maxSpanCells
	s = newDocumentSpellerIn(doc, spanCells, true, budget)
	if err := s.settle(); err != nil {
		return nil, err
	}
	if budget.err != nil {
		return nil, budget.err
	}
	return s, nil
}

// cutBlocks is the ids of every block inside each top-level block of s that is the stop's
// (blockSpeller.stoppedShort), nil where no stop cut s's search short.
func cutBlocks(s *documentSpeller) map[string]bool {
	if !s.budget.stopped {
		return nil
	}
	var cut map[string]bool
	for index, b := range s.blocks {
		if b == nil || !b.stoppedShort() {
			continue
		}
		Walk(s.doc.Children[index], func(node *Node) bool {
			if id := node.ID(); id != "" {
				if cut == nil {
					cut = make(map[string]bool)
				}
				cut[id] = true
			}
			return true
		})
	}
	return cut
}

// Render is doc's rendering with its offsets and layout (ValidDocument.RenderWithLayout), its search
// made through s within form's place.
func (s *Spellings) Render(form Form, doc ValidDocument) (string, []BlockOffset, *Layout, error) {
	r, err := renderDocumentIn(doc.doc, maxSpanCells, false, true, s.searcher(form))
	if err != nil {
		return "", nil, nil, err
	}
	return r.b.String(), slices.Clone(r.blockOffsets), r.layout.clone(), nil
}

// NearestLosses is NearestLosses of doc, its search made through s within form's place, with the
// search's failure, a lookup-only view's *NeedsSpelling among them, where NearestLosses answers no
// loss.
func (s *Spellings) NearestLosses(form Form, doc *Node) ([]Loss, error) {
	return nearestLossesIn(doc, s.searcher(form))
}

// LossyAsBaseBytes is LossyAsBaseBytes of tree, its search made through s within form's place.
func (s *Spellings) LossyAsBaseBytes(form Form, tree *Node) (string, error) {
	return lossyAsBaseBytesIn(tree, s.searcher(form))
}

// RefuseMisreadWrite is RefuseMisreadWrite of before and after, its searches made through s within
// form's place.
func (s *Spellings) RefuseMisreadWrite(form Form, before, after *Node) error {
	misread, err := newMisreadIn(before, after, 0, s.searcher(form))
	return refuseMisread(misread, nil, err)
}

// NewMisread is NewMisread of before and after, its searches made through s within form's place.
func (s *Spellings) NewMisread(form Form, before, after *Node) (string, error) {
	found, err := newMisreadIn(before, after, maxSpanCells, s.searcher(form))
	return found.reason, err
}

// RefuseMisreadStored is RefuseMisreadStored of markdown, the text a write stores as after, over
// before stored as previous, its searches made through s within form's place. A lookup-only view's
// *NeedsSpelling is its error.
func (s *Spellings) RefuseMisreadStored(form Form, before *Node, previous string, after *Node, markdown string) (StoredVerdict, error) {
	return refuseMisreadStoredIn(before, previous, after, markdown, s.searcher(form))
}

// blockReadBack is one read-back of a block a write's Spellings keeps (Spellings.ReadBackBlock): a
// copy of the block and what it read back as, whose tree's ids the parse minted.
type blockReadBack struct {
	block *Node
	read  BlockReadBack
}

// ReadBackBlock is ReadBackBlock of block, its search made through s within form's place and its
// answer kept, so a repeat of an equal block (spellsAlike) answers a copy of the same read-back, ids
// and all. A lookup-only view's *NeedsSpelling is both verdicts, as a refusal is, and is not kept.
func (s *Spellings) ReadBackBlock(form Form, block *Node) BlockReadBack {
	m := s.shared()
	for _, kept := range m.readBacks {
		if spellsAlike(kept.block, block) {
			read := kept.read
			read.Block = cloneNode(read.Block)
			return read
		}
	}
	read := readBackBlockIn(block, s.searcher(form))
	if need := (*NeedsSpelling)(nil); errors.As(read.Read, &need) {
		return read
	}
	kept := read
	kept.Block = cloneNode(read.Block)
	m.readBacks = append(m.readBacks, blockReadBack{block: cloneNode(block), read: kept})
	return read
}

// agreedTree is one AgreeWithReadBack a write's Spellings keeps: copies of its documents, its other
// arguments, and a copy of its answer.
type agreedTree struct {
	before, doc *Node
	first, last int
	halves      bool
	out         *Node
}

// AgreeWithReadBack is AgreeWithReadBack of doc over before, its searches made through s within
// form's place and its answer kept by all its arguments, block ids compared, so a repeat answers a
// copy of the same tree. A lookup-only view's *NeedsSpelling is its error, and is not kept.
func (s *Spellings) AgreeWithReadBack(form Form, before, doc *Node, first, last int, halves bool) (*Node, error) {
	m := s.shared()
	for _, kept := range m.agreed {
		if kept.first == first && kept.last == last && kept.halves == halves && kept.doc.EqualWithBlockIDs(doc) && kept.before.EqualWithBlockIDs(before) {
			return cloneNode(kept.out), nil
		}
	}
	out, err := agreeWithReadBackIn(before, doc, first, last, halves, s.searcher(form))
	if err != nil {
		return nil, err
	}
	m.agreed = append(m.agreed, agreedTree{before: cloneNode(before), doc: cloneNode(doc), first: first, last: last, halves: halves, out: cloneNode(out)})
	return out, nil
}

// clone is a copy of l that shares nothing with it, nil for nil.
func (l *Layout) clone() *Layout {
	if l == nil {
		return nil
	}
	c := *l
	c.ends, c.flags = slices.Clone(l.ends), slices.Clone(l.flags)
	return &c
}
