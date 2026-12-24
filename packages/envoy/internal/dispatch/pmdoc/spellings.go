package pmdoc

// Spellings is the spellings one write makes (Form.Spell), so that the write spells each of its
// trees once: a tree spelled again in the same form, its room included, is given the first
// spelling where it is the tree first spelled, node for node with each node's block id and the
// rung its markdown wrote it at (its seed, source), all of which a spelling turns on. It compares
// against a copy of each tree it spelled, so a write that changes a tree in place spells it again.
// A spelling given again shares its slices and its layout with the first, which no write changes.
// It keeps as well each search the write's other renders make (searcher) and each parse or stamp
// of block ids the write makes (writeParse, stampedIDs), so that a write made again under its
// owner's lock through a view that makes no search (LookupOnly) searches nothing and mints the same
// ids, and each read of a rendering or of the write's markdown it makes, which every reader of the
// same bytes in the write shares (writeMemo.read). The zero Spellings is empty, and one Spellings is
// one write's: it is not safe for concurrent use.
type Spellings struct {
	memo *writeMemo
	// lookupOnly answers a search the memo lacks with *NeedsSpelling instead of making it.
	lookupOnly bool
}

// writeMemo is what one write's Spellings keeps, which its lookup-only views share.
type writeMemo struct {
	spelled  []spelledTree
	searched []*searchedRender
	// stopped is how many of searched a stop at the work bound or the deadline cut short.
	stopped   int
	parses    []*writeParse
	reads     []*sharedRead
	stamps    []stampedIDs
	readBacks []blockReadBack
	agreed    []agreedTree
}

// shared is s's memo, made where s has none yet.
func (s *Spellings) shared() *writeMemo {
	if s.memo == nil {
		s.memo = &writeMemo{}
	}
	return s.memo
}

// spelledTree is one spelling of Spellings: the form and a copy of the tree it spelled, and whether
// the spelling's tree was the tree given (Spell's tree where nothing of it is lost), which the
// tree given again stands in for.
type spelledTree struct {
	form     Form
	tree     *Node
	given    bool
	spelling DocumentSpelling
}

// Spell is form's spelling of tree (Form.Spell), the one s made already of the same tree in the
// same form where s made it. A tree holding no candidate is spelled each time, which renders
// nothing, and a spelling that fails is not kept. A lookup-only view (LookupOnly) answers a tree
// holding a candidate that s did not spell with *NeedsSpelling.
func (s *Spellings) Spell(form Form, tree *Node) (DocumentSpelling, error) {
	return s.spell(nil, form, tree)
}

// SpellBeside is Spell sharing its settle and its whole reading with write, the Spellings of the
// write the spelling is made for, which keeps none of s's spellings: where write keeps the settle
// of a search of the same tree within the same place that stands for the spelling's own, the
// spelling takes it (spellBudget.settledBefore), and otherwise it leaves its own settle in write
// for a search of the same tree still to come, where that settle stands for the search's
// (spellBudget.leaveSettle); and it reads its rendering whole through write's reads
// (writeMemo.read). A settle taken so finished earlier in the same place.
func (s *Spellings) SpellBeside(write *Spellings, form Form, tree *Node) (DocumentSpelling, error) {
	return s.spell(write.shared(), form, tree)
}

// spell is Spell sharing with write, the memo of the write's Spellings, where it is not nil
// (SpellBeside).
func (s *Spellings) spell(write *writeMemo, form Form, tree *Node) (DocumentSpelling, error) {
	if spelling, ok := s.Lookup(form, tree); ok {
		return spelling, nil
	}
	if s.lookupOnly {
		if given := form.Tree(tree); given != nil && HoldsCandidate(given) {
			return DocumentSpelling{}, &NeedsSpelling{spell: true, form: form.In(nil), tree: cloneNode(tree)}
		}
		return form.Spell(tree)
	}
	kept := treeCopy{of: tree}
	spelling, err := form.spell(tree, write, &kept)
	if err != nil || !spelling.Rendered {
		return spelling, err
	}
	m := s.shared()
	m.spelled = append(m.spelled, spelledTree{form: form.In(nil), tree: kept.get(), given: spelling.Tree == tree, spelling: spelling})
	return spelling, nil
}

// treeCopy is a copy of the tree of, made once for every memo that keeps one, each of which only
// compares it.
type treeCopy struct {
	of, copy *Node
}

func (c *treeCopy) get() *Node {
	if c.copy == nil {
		c.copy = cloneNode(c.of)
	}
	return c.copy
}

// Lookup is the spelling s made already of tree in form, its place aside (Spell), and whether s
// made one: it spells nothing.
func (s *Spellings) Lookup(form Form, tree *Node) (DocumentSpelling, bool) {
	if s.memo == nil {
		return DocumentSpelling{}, false
	}
	form = form.In(nil)
	for _, spelled := range s.memo.spelled {
		if spelled.form == form && spellsAlike(spelled.tree, tree) {
			spelling := spelled.spelling
			if spelled.given {
				spelling.Tree = tree
			}
			return spelling, true
		}
	}
	return DocumentSpelling{}, false
}

// Spelled is how many trees s spelled, each holding a candidate: a spelling given again is not
// counted.
func (s *Spellings) Spelled() int {
	if s.memo == nil {
		return 0
	}
	return len(s.memo.spelled)
}

// LookupOnly is a view of s that shares its memo and makes no search: a spelling or a searching
// render the memo lacks answers *NeedsSpelling, which Fill makes. A parse or a stamp of block ids
// the memo lacks is still made and kept, since neither searches.
func (s *Spellings) LookupOnly() *Spellings {
	return &Spellings{memo: s.shared(), lookupOnly: true}
}

// NeedsSpelling is a lookup-only view's answer to a search its memo lacks (LookupOnly): a tree's
// spelling in a form, or the search of a render of a tree. Fill makes it.
type NeedsSpelling struct {
	// spell says it is form's spelling of tree (Spellings.Spell), and otherwise the search a render
	// of tree with tables' spans adding at most spanCells cells makes (searcher).
	spell     bool
	form      Form
	tree      *Node
	spanCells int
}

func (n *NeedsSpelling) Error() string {
	if n.spell {
		return "pmdoc: the write's spellings hold no spelling of this tree in its form; spell it within a place (Spellings.Fill)"
	}
	return "pmdoc: the write's spellings hold no search of this tree's rendering; make it within a place (Spellings.Fill)"
}

// Fill makes the search need names within form's place, stopped at its work bound and at the
// place's deadline, and keeps it in s, so the call that answered need answers from s next time. A
// spelling keeps need's form, room and all, and takes only form's place. It searches on a
// lookup-only view too.
func (s *Spellings) Fill(need *NeedsSpelling, form Form) error {
	full := &Spellings{memo: s.shared()}
	if need.spell {
		_, err := full.Spell(need.form.In(form.Place()), need.tree)
		return err
	}
	_, err := full.searcher(form).settled(need.tree, need.spanCells)
	return err
}

// spellsAlike reports whether Spell writes b as it writes a: the same document, block ids included
// (EqualWithBlockIDs), with each node seeded at the same rungs.
func spellsAlike(a, b *Node) bool {
	return equalNode(a, b, func(x, y *Node) bool { return x.source == y.source && attrsEqual(x.Attrs, y.Attrs) })
}
