package pmdoc

import (
	"errors"
	"maps"
	"slices"
)

type searcher struct {
	s    *Spellings
	form Form
}

func (s *Spellings) searcher(form Form) *searcher {
	return &searcher{s: s, form: form}
}

func (q *searcher) reads() *writeMemo {
	if q == nil {
		return nil
	}
	return q.s.shared()
}

type searchedRender struct {
	tree      *Node
	spanCells int
	speller   *documentSpeller
	cut       map[string]bool
}

func (q *searcher) settled(doc *Node, spanCells int) (*searchedRender, error) {
	m := q.s.shared()
	if searched := m.searchedOf(doc, spanCells); searched != nil {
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

func (m *writeMemo) searchedOf(doc *Node, spanCells int) *searchedRender {
	if m == nil {
		return nil
	}
	for _, searched := range m.searched {
		if searched.spanCells == spanCells && spellsAlike(searched.tree, doc) {
			return searched
		}
	}
	return nil
}

func (u *spellBudget) settlesAlike() bool {
	return u.write != nil && u.bound == 0 && u.tree != nil && u.work == 0 && u.readings == 0 && !u.stopped &&
		!u.unread && !u.firstChoice && !u.hold && !u.stopsAtDeadline && !u.inexact && !u.measured &&
		(slowSpellings.Load() <= 0 || u.place == nil) && !u.pastDeadline()
}

func (u *spellBudget) settledBefore(searched *searchedRender, tree *Node, room int) *documentSpeller {
	if searched == nil {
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

func (u *spellBudget) countedAs(from *spellBudget, tree *Node) {
	counted := *from
	counted.spellGuard, counted.place, counted.deadline = u.spellGuard, u.place, u.deadline
	counted.write = u.write
	counted.stopsAtDeadline = u.stopsAtDeadline
	counted.slowPending = u.slowPending && from.readings == 0
	counted.seen = maps.Clone(from.seen)
	if counted.tree != nil {
		counted.tree = tree
	}
	*u = counted
}

func (q *searcher) cut(doc *Node, spanCells int) map[string]bool {
	if q == nil || q.s.memo == nil || q.s.memo.stopped == 0 {
		return nil
	}
	if searched := q.s.memo.searchedOf(doc, spanCells); searched != nil {
		return searched.cut
	}
	return nil
}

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

func (l *Layout) clone() *Layout {
	if l == nil {
		return nil
	}
	c := *l
	c.ends, c.flags = slices.Clone(l.ends), slices.Clone(l.flags)
	return &c
}
